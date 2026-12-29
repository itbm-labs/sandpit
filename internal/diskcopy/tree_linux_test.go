package diskcopy

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// treeText returns one line for each entry under dir: the type, the mode,
// the owner, the size, the time, the link number, the attributes and the
// content.
func treeText(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	links := map[uint64]int{}
	err := filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		var st unix.Stat_t
		if err := unix.Lstat(p, &st); err != nil {
			return err
		}
		fmt.Fprintf(&b, "%s mode=%o owner=%d:%d mtime=%d.%d", rel, st.Mode, st.Uid, st.Gid, st.Mtim.Sec, st.Mtim.Nsec)
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFREG:
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			fmt.Fprintf(&b, " size=%d data=%q", st.Size, strings.Trim(string(data), "\x00"))
			if st.Nlink > 1 {
				if links[st.Ino] == 0 {
					links[st.Ino] = len(links) + 1
				}
				fmt.Fprintf(&b, " link=%d", links[st.Ino])
			}
		case unix.S_IFLNK:
			l, err := os.Readlink(p)
			if err != nil {
				return err
			}
			fmt.Fprintf(&b, " target=%q", l)
		}
		names, err := xattrNames(p, unix.Llistxattr)
		if err != nil {
			return err
		}
		for _, n := range names {
			buf := make([]byte, 256)
			k, err := unix.Lgetxattr(p, n, buf)
			if err != nil {
				return err
			}
			fmt.Fprintf(&b, " %s=%q", n, buf[:k])
		}
		b.WriteByte('\n')
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// write writes a file. parent makes its folder first.
func write(t *testing.T, p, data string, parent ...bool) {
	t.Helper()
	if len(parent) > 0 {
		mkdir(t, filepath.Dir(p))
	}
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

// makeTree makes a folder with each type of entry that a user can make.
func makeTree(t *testing.T, dir string) {
	t.Helper()
	mkdir(t, filepath.Join(dir, "a/b/c"))
	mkdir(t, filepath.Join(dir, "empty"))
	write(t, filepath.Join(dir, "a/one"), "one")
	write(t, filepath.Join(dir, "a/b/two"), "two")
	write(t, filepath.Join(dir, "a/b/none"), "")
	if err := os.Link(filepath.Join(dir, "a/one"), filepath.Join(dir, "a/b/c/hard")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(dir, "a/link")); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(dir, "a/fifo"), 0o640); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(dir, "sparse"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(8 << 20); err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("middle"), 4<<20); err != nil {
		t.Fatal(err)
	}
	if err := unix.Setxattr(filepath.Join(dir, "a"), "user.overlay.opaque", []byte("y"), 0); err != nil && !errors.Is(err, unix.ENOTSUP) {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "a/b/two"), 0o4755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(dir, "a/b"), time.Unix(1000, 5), time.Unix(2000, 7)); err != nil {
		t.Fatal(err)
	}
	// Linux lets each user make a whiteout.
	if err := unix.Mknod(filepath.Join(dir, "whiteout"), unix.S_IFCHR|0o600, 0); err != nil && !errors.Is(err, unix.EPERM) {
		t.Fatal(err)
	}
	if os.Getuid() == 0 {
		if err := os.Lchown(filepath.Join(dir, "a/link"), 1234, 1235); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(filepath.Join(dir, "a/b/none"), 1236, 1237); err != nil {
			t.Fatal(err)
		}
	}
}

func allocatedKiB(t *testing.T, p string) int64 {
	t.Helper()
	var st unix.Stat_t
	if err := unix.Stat(p, &st); err != nil {
		t.Fatal(err)
	}
	return st.Blocks / 2
}

func TestCopyTree(t *testing.T) {
	src, dst := filepath.Join(t.TempDir(), "src"), filepath.Join(t.TempDir(), "dst")
	makeTree(t, src)
	var last int64
	res, err := CopyTrees(t.Context(), []Tree{{src, dst}}, Options{NoClone: true, Progress: func(n int64) { last = n }})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := treeText(t, dst), treeText(t, src); got != want {
		t.Errorf("the copy is\n%s\nwant\n%s", got, want)
	}
	if res.Cloned || res.Files < 11 || res.Bytes < 6 || last > res.Bytes {
		t.Errorf("result %+v, last report %d", res, last)
	}
	if a, b := allocatedKiB(t, filepath.Join(src, "sparse")), allocatedKiB(t, filepath.Join(dst, "sparse")); b > a+64 {
		t.Errorf("the copy of the sparse file uses %d KiB, the source %d KiB", b, a)
	}
	if _, err := CopyTrees(t.Context(), []Tree{{src, dst}}, Options{}); err == nil {
		t.Error("a copy over a folder that exists gives no error")
	}
}

// TestCopyTreeLive changes the source between the two passes in each way
// that a program can. A tmpfs keeps the change time of a file when a program
// writes to a mapped page again, so the copy must not trust the time there.
func TestCopyTreeLive(t *testing.T) {
	t.Run("disk", func(t *testing.T) { testCopyTreeLive(t, t.TempDir()) })
	t.Run("tmpfs", func(t *testing.T) {
		const shm = "/dev/shm"
		var fs unix.Statfs_t
		if err := unix.Statfs(shm, &fs); err != nil || fs.Type != unix.TMPFS_MAGIC {
			t.Skipf("%s is not a tmpfs: %v", shm, err)
		}
		dir, err := os.MkdirTemp(shm, "sandpit-diskcopy-*")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		testCopyTreeLive(t, dir)
	})
}

func testCopyTreeLive(t *testing.T, dir string) {
	src, dst := filepath.Join(dir, "src"), filepath.Join(t.TempDir(), "dst")
	makeTree(t, src)
	mkdir(t, filepath.Join(src, "swap1/in"))
	mkdir(t, filepath.Join(src, "swap2/in"))
	write(t, filepath.Join(src, "swap1/in/f"), "11")
	write(t, filepath.Join(src, "swap2/in/f"), "22")
	write(t, filepath.Join(src, "gone"), "x")
	mkdir(t, filepath.Join(src, "gonedir/sub"))
	write(t, filepath.Join(src, "gonedir/sub/f"), "x")
	write(t, filepath.Join(src, "tofile/f"), "x", true)
	write(t, filepath.Join(src, "todir"), "x")
	mapped := filepath.Join(src, "mapped")
	write(t, mapped, strings.Repeat("m", 4096))
	mf, err := os.OpenFile(mapped, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer mf.Close()
	mem, err := unix.Mmap(int(mf.Fd()), 0, 4096, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Munmap(mem)
	mem[0] = 'A' // The page is dirty and can be written with no fault now.
	// Each change time is older than the slack of the clock.
	time.Sleep(clockSlack + 200*time.Millisecond)

	resumed := false
	pause := func(context.Context) (func(), error) {
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		mt := time.Unix(5000, 0)
		must(os.Chtimes(filepath.Join(src, "a/one"), mt, mt))
		write(t, filepath.Join(src, "a/one"), "ONE") // both hard links
		must(os.Chtimes(filepath.Join(src, "a/one"), mt, mt))
		must(os.Rename(filepath.Join(src, "swap1"), filepath.Join(src, "tmp")))
		must(os.Rename(filepath.Join(src, "swap2"), filepath.Join(src, "swap1")))
		must(os.Rename(filepath.Join(src, "tmp"), filepath.Join(src, "swap2")))
		must(os.Remove(filepath.Join(src, "gone")))
		must(os.RemoveAll(filepath.Join(src, "gonedir")))
		must(os.RemoveAll(filepath.Join(src, "tofile")))
		write(t, filepath.Join(src, "tofile"), "file now")
		must(os.Remove(filepath.Join(src, "todir")))
		write(t, filepath.Join(src, "todir/f"), "folder now", true)
		must(os.Link(filepath.Join(src, "a/b/two"), filepath.Join(src, "newlink")))
		must(os.Chmod(filepath.Join(src, "a/b/none"), 0o400))
		must(unix.Mkfifo(filepath.Join(src, "newfifo"), 0o600))
		_ = unix.Removexattr(filepath.Join(src, "a"), "user.overlay.opaque")
		mem[1] = 'B'
		return func() { resumed = true }, nil
	}
	res, err := CopyTrees(t.Context(), []Tree{{src, dst}}, Options{Pause: pause, NoClone: true})
	if err != nil {
		t.Fatal(err)
	}
	if !resumed || res.Paused <= 0 {
		t.Errorf("resumed %v, result %+v", resumed, res)
	}
	if got, want := treeText(t, dst), treeText(t, src); got != want {
		t.Errorf("the copy is\n%s\nwant\n%s", got, want)
	}
}

// TestCopyTreeFile copies a tree that is one regular file, as a shadow file
// is, and that changes between the two passes.
func TestCopyTreeFile(t *testing.T) {
	src, dst := filepath.Join(t.TempDir(), "0"), filepath.Join(t.TempDir(), "0")
	write(t, src, "first")
	pause := func(context.Context) (func(), error) {
		write(t, src, "second")
		return func() {}, os.Chmod(src, 0o400)
	}
	if _, err := CopyTrees(t.Context(), []Tree{{src, dst}}, Options{Pause: pause}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(dst); err != nil || fi.Mode() != 0o400 || string(data) != "second" {
		t.Errorf("the copy has %q, %v %v", data, fi.Mode(), err)
	}
	link := filepath.Join(t.TempDir(), "0")
	if err := os.Symlink(src, link); err != nil {
		t.Fatal(err)
	}
	if _, err := CopyTrees(t.Context(), []Tree{{link, filepath.Join(t.TempDir(), "0")}}, Options{}); err == nil {
		t.Error("the copy of a symbolic link gives no error")
	}
}

// TestCopyTreeErrors checks that the copy lets the sandbox continue after
// each error.
func TestCopyTreeErrors(t *testing.T) {
	src := filepath.Join(t.TempDir(), "src")
	makeTree(t, src)
	bad := errors.New("no answer")
	_, err := CopyTrees(t.Context(), []Tree{{src, filepath.Join(t.TempDir(), "d")}}, Options{Pause: func(context.Context) (func(), error) { return nil, bad }})
	if !errors.Is(err, bad) {
		t.Errorf("error %v, want %v", err, bad)
	}
	ctx, cancel := context.WithCancel(t.Context())
	resumed := false
	_, err = CopyTrees(ctx, []Tree{{src, filepath.Join(t.TempDir(), "d")}}, Options{Pause: func(context.Context) (func(), error) {
		cancel()
		return func() { resumed = true }, nil
	}})
	if !errors.Is(err, context.Canceled) || !resumed {
		t.Errorf("error %v, resumed %v", err, resumed)
	}
	if _, err := CopyTrees(t.Context(), []Tree{{filepath.Join(src, "a/link"), filepath.Join(t.TempDir(), "d")}}, Options{}); err == nil {
		t.Error("a source that is a link gives no error")
	}
}

// TestCopyTreeFolderGone checks that a folder that the guest removes after the
// copy opened it does not stop the first pass. In the second pass, nothing
// writes to the tree, so it is an error there.
func TestCopyTreeFolderGone(t *testing.T) {
	for _, live := range []bool{true, false} {
		dirs := map[string]int{"src": 0, "dst": 0}
		for name := range dirs {
			dir := filepath.Join(t.TempDir(), name)
			mkdir(t, dir)
			fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer unix.Close(fd)
			dirs[name] = fd
			if name == "src" {
				if err := os.Remove(dir); err != nil {
					t.Fatal(err)
				}
			}
		}
		c := &treeCopy{ctx: t.Context(), live: live}
		f, err := c.dir(dirs["src"], dirs["dst"], "x", nil, 1)
		if live && (err != nil || f == nil) || !live && !errors.Is(err, unix.ENOENT) {
			t.Errorf("live %v: the folder %v, the error %v", live, f, err)
		}
	}
}

// TestCopyTreeBusy copies a tree while a writer changes it. The copy must
// have the state of the pause.
func TestCopyTreeBusy(t *testing.T) {
	src, dst := filepath.Join(t.TempDir(), "src"), filepath.Join(t.TempDir(), "dst")
	mkdir(t, src)
	for i := range 200 {
		mkdir(t, filepath.Join(src, fmt.Sprintf("d%d", i%20)))
		write(t, filepath.Join(src, fmt.Sprintf("d%d/f%d", i%20, i)), "start")
	}
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			dir := filepath.Join(src, fmt.Sprintf("d%d", i%20))
			switch i % 5 {
			case 0:
				_ = os.WriteFile(filepath.Join(dir, "new"), []byte(fmt.Sprint(i)), 0o644)
			case 1:
				_ = os.Rename(filepath.Join(src, fmt.Sprintf("d%d/new", (i-1)%20)), filepath.Join(dir, "moved"))
			case 2:
				_ = os.RemoveAll(filepath.Join(src, "tree"))
				_ = os.MkdirAll(filepath.Join(src, "tree/x/y"), 0o755)
			case 3:
				_ = os.WriteFile(filepath.Join(src, "tree/x/y/f"), []byte(fmt.Sprint(i)), 0o644)
			case 4:
				_ = os.Rename(dir, dir+".old")
				_ = os.Rename(dir+".old", dir)
			}
		}
	}()
	_, err := CopyTrees(t.Context(), []Tree{{src, dst}}, Options{NoClone: true, Pause: func(context.Context) (func(), error) {
		close(stop)
		<-stopped
		return func() {}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := treeText(t, dst), treeText(t, src); got != want {
		t.Errorf("the copy is\n%s\nwant\n%s", got, want)
	}
}
