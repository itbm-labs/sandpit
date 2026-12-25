package cover

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// fuseFS is a small FUSE file system with one file ".env" in its root
// folder, as a virtio-fs share has it. replace gives the file a new inode,
// as a program of the host does when it renames another file over .env. The
// kernel gets no event for this.
type fuseFS struct {
	fd int
	mu sync.Mutex
	// version is the version of the file: its inode is 100+version, and its
	// content is "SECRET=<version>".
	version uint64
	// valid is the lifetime of a name in the kernel.
	valid time.Duration
	// lookups counts the look-ups of the kernel.
	lookups int
}

// mountFUSE mounts a fuseFS at dir.
func mountFUSE(t *testing.T, dir string, valid time.Duration) *fuseFS {
	t.Helper()
	fd, err := unix.Open("/dev/fuse", unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Skipf("no FUSE here: %v", err)
	}
	opts := fmt.Sprintf("fd=%d,rootmode=40000,user_id=0,group_id=0", fd)
	if err := unix.Mount("test", dir, "fuse", unix.MS_NOSUID|unix.MS_NODEV, opts); err != nil {
		unix.Close(fd)
		t.Skipf("cannot mount a FUSE file system: %v", err)
	}
	f := &fuseFS{fd: fd, version: 1, valid: valid}
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.serve()
	}()
	t.Cleanup(func() {
		_ = unix.Unmount(dir, unix.MNT_DETACH)
		<-done
		unix.Close(fd)
	})
	return f
}

func (f *fuseFS) replace() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.version++
}

func (f *fuseFS) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lookups
}

func (f *fuseFS) serve() {
	buf := make([]byte, 1<<20)
	for {
		n, err := unix.Read(f.fd, buf)
		if errors.Is(err, unix.EINTR) || errors.Is(err, unix.ENOENT) {
			continue
		}
		if err != nil || n < 40 {
			return // The file system is unmounted.
		}
		le := binary.LittleEndian
		op, unique, node, in := le.Uint32(buf[4:]), le.Uint64(buf[8:]), le.Uint64(buf[16:]), buf[40:n]
		body, errno := f.answer(op, node, in)
		if body == nil && errno == 0 {
			continue // The request wants no answer.
		}
		out := binary.LittleEndian.AppendUint32(nil, uint32(16+len(body)))
		out = le.AppendUint32(out, uint32(-int32(errno)))
		out = le.AppendUint64(out, unique)
		_, _ = unix.Write(f.fd, append(out, body...))
	}
}

func put(vs ...any) []byte {
	var b bytes.Buffer
	for _, v := range vs {
		_ = binary.Write(&b, binary.LittleEndian, v)
	}
	return b.Bytes()
}

// attr returns the attributes of a node: 1 is the root folder.
func (f *fuseFS) attr(node uint64) []byte {
	mode, size := uint32(unix.S_IFREG|0o644), uint64(len(f.content()))
	if node == 1 {
		mode, size = unix.S_IFDIR|0o755, 0
	}
	return put(node, size, uint64(0), [3]uint64{}, [3]uint32{}, mode, uint32(1), [2]uint32{}, uint32(0), uint32(4096), uint32(0))
}

func (f *fuseFS) content() string { return fmt.Sprintf("SECRET=%d", f.version) }

func (f *fuseFS) answer(op uint32, node uint64, in []byte) ([]byte, unix.Errno) {
	f.mu.Lock()
	defer f.mu.Unlock()
	sec, nsec := uint64(f.valid/time.Second), uint32(f.valid%time.Second)
	switch op {
	case 26: // INIT
		return put(uint32(7), uint32(31), uint32(0), uint32(0), uint16(0), uint16(0), uint32(4096), [10]uint32{}), 0
	case 1: // LOOKUP
		f.lookups++
		if string(bytes.TrimRight(in, "\x00")) != ".env" {
			return nil, unix.ENOENT
		}
		id := 100 + f.version
		return append(put(id, uint64(0), sec, sec, nsec, nsec), f.attr(id)...), 0
	case 3: // GETATTR
		return append(put(sec, nsec, uint32(0)), f.attr(node)...), 0
	case 14, 27: // OPEN, OPENDIR
		return put(uint64(0), uint32(1), uint32(0)), 0 // FOPEN_DIRECT_IO
	case 15: // READ
		data := []byte(f.content())
		if off := binary.LittleEndian.Uint64(in[8:]); off >= uint64(len(data)) {
			data = nil
		}
		return append([]byte{}, data...), 0
	case 17: // STATFS
		return put([5]uint64{}, uint32(4096), uint32(255), uint32(4096), [7]uint32{}), 0
	case 18, 29, 25: // RELEASE, RELEASEDIR, FLUSH
		return []byte{}, 0
	case 2, 42, 36: // FORGET, BATCH_FORGET, INTERRUPT
		return nil, 0
	}
	return nil, unix.ENOSYS
}

// TestCoverFUSE checks the shadow over a file in a virtio-fs share: the
// guest kernel gets no event for a change of the host.
func TestCoverFUSE(t *testing.T) {
	if !inNamespace(t) {
		return
	}
	setup := func(t *testing.T, valid time.Duration) (*fuseFS, *Cover, func() string) {
		base := t.TempDir()
		dir, data := filepath.Join(base, "share"), filepath.Join(base, "0")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(data, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		f := mountFUSE(t, dir, valid)
		root, err := unix.Open(dir, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { unix.Close(root) })
		read := func() string {
			b, err := os.ReadFile(filepath.Join(dir, ".env"))
			if err != nil {
				return err.Error()
			}
			return string(b)
		}
		if got := read(); got != "SECRET=1" {
			t.Fatalf("the file = %q", got)
		}
		c, err := New(root, Item{Path: ".env", File: true}, data)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.Close)
		if st, err := c.Ensure(false, nil); err != nil || st != Mounted {
			t.Fatalf("Ensure = %d, %v", st, err)
		}
		if got := read(); got != "" {
			t.Fatalf("the shadow = %q", got)
		}
		return f, c, read
	}

	// The lifetime of the name ends, and a program of the sandbox is the
	// first to look: it sees the file of the host. This is the reason for
	// Options.Revalidate.
	t.Run("no keeper", func(t *testing.T) {
		f, _, read := setup(t, 10*time.Millisecond)
		f.replace()
		time.Sleep(50 * time.Millisecond)
		if got := read(); got != "SECRET=2" {
			t.Errorf("the file = %q, want the file of the host", got)
		}
	})
	t.Run("revalidate", func(t *testing.T) {
		f, c, read := setup(t, time.Hour)
		for i := range 3 {
			f.replace()
			if got := read(); got != "" {
				t.Fatalf("the kernel knows the name, but the file = %q", got)
			}
			if st, err := c.Ensure(false, nil); err != nil || st != Kept {
				t.Fatalf("%d: Ensure with no revalidate = %d, %v", i, st, err)
			}
			n := f.count()
			if st, err := c.Ensure(true, nil); err != nil || st != Mounted {
				t.Fatalf("%d: Ensure = %d, %v", i, st, err)
			}
			if f.count() == n {
				t.Error("the kernel did not ask for the name")
			}
			if got := read(); got != "" {
				t.Fatalf("the file = %q", got)
			}
			if st, err := c.Ensure(true, nil); err != nil || st != Kept {
				t.Fatalf("%d: the second Ensure = %d, %v", i, st, err)
			}
		}
	})
}

// TestCoverOverlayOnFUSE checks a shadow in the review overlay of a microVM:
// the lower layer is a virtio-fs share.
func TestCoverOverlayOnFUSE(t *testing.T) {
	if !inNamespace(t) {
		return
	}
	base := t.TempDir()
	if err := unix.Mount("tmpfs", base, "tmpfs", 0, ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Unmount(base, unix.MNT_DETACH) })
	for _, d := range []string{"lower", "upper", "work", "merged"} {
		if err := os.Mkdir(filepath.Join(base, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	data := filepath.Join(base, "0")
	if err := os.WriteFile(data, []byte("OWN=1"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := mountFUSE(t, filepath.Join(base, "lower"), 10*time.Millisecond)
	merged := filepath.Join(base, "merged")
	opts := fmt.Sprintf("userxattr,lowerdir=%s/lower,upperdir=%s/upper,workdir=%s/work", base, base, base)
	if err := unix.Mount("overlay", merged, "overlay", 0, opts); err != nil {
		t.Skipf("no overlay on FUSE here: %v", err)
	}
	t.Cleanup(func() { _ = unix.Unmount(merged, unix.MNT_DETACH) })
	// Stage 0 makes the first mount, not the Cover.
	if err := unix.Mount(data, filepath.Join(merged, ".env"), "", unix.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	root, err := unix.Open(merged, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(root) })
	read := func() string {
		b, err := os.ReadFile(filepath.Join(merged, ".env"))
		if err != nil {
			return err.Error()
		}
		return string(b)
	}
	drops := 0
	c, err := New(root, Item{Path: ".env", File: true, Drop: func() error {
		drops++
		return unix.Mount("", merged, "", unix.MS_REMOUNT, "")
	}}, filepath.Join(merged, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	if st, err := c.Ensure(true, nil); err != nil || st != Kept {
		t.Fatalf("the first Ensure = %d, %v", st, err)
	}
	for i := range 3 {
		f.replace()
		time.Sleep(30 * time.Millisecond)
		if got := read(); !strings.Contains(got, "stale") {
			t.Errorf("%d: the file after the change of the host = %q; does the kernel need Item.Drop?", i, got)
		}
		if st, err := c.Ensure(true, nil); err != nil || st != Mounted {
			t.Fatalf("%d: Ensure = %d, %v", i, st, err)
		}
		if got := read(); got != "OWN=1" {
			t.Errorf("%d: the file = %q", i, got)
		}
		if drops != i+1 {
			t.Errorf("%d: %d drops", i, drops)
		}
	}
}
