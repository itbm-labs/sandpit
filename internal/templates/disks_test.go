package templates

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"

	"github.com/itbm-labs/sandpit/internal/waittest"
)

// fakeBuilder is a DiskBuilder for the tests. It writes a marker into the
// disk file and records its calls.
type fakeBuilder struct {
	mu     sync.Mutex
	calls  int
	layers [][]Layer
	// started gets a value when a build starts, when it is set. It must
	// have a buffer.
	started chan struct{}
	// block makes a build wait until it is closed or the context ends.
	block chan struct{}
	// after runs on the disk file after the write.
	after func(dst string) error
}

const diskMarker = "sandpit test disk"

func (b *fakeBuilder) BuildDisk(ctx context.Context, layers []Layer, dst string) error {
	b.mu.Lock()
	b.calls++
	b.layers = append(b.layers, slices.Clone(layers))
	b.mu.Unlock()
	if b.started != nil {
		b.started <- struct{}{}
	}
	if b.block != nil {
		select {
		case <-b.block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f, err := os.OpenFile(dst, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	if _, err := f.WriteAt([]byte(diskMarker), 0); err != nil {
		f.Close()
		return err
	}
	if _, err := f.WriteAt([]byte(diskMarker), 1<<20); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if b.after != nil {
		return b.after(dst)
	}
	return nil
}

func (b *fakeBuilder) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls
}

// diskFiles returns the names in the folder of the base disks.
func diskFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dir, "disks"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// wantDiskSize returns the expected length of the base disk of img.
func wantDiskSize(t *testing.T, img v1.Image) int64 {
	t.Helper()
	mf, err := img.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	var sum int64
	for _, l := range mf.Layers {
		sum += l.Size
	}
	size := 2<<30 + 4*sum
	return (size + 1<<20 - 1) / (1 << 20) * (1 << 20)
}

func hexOf(digest string) string { return strings.TrimPrefix(digest, "sha256:") }

// readHead reads the first n bytes of a file. A base disk is too large to
// read whole.
func readHead(t *testing.T, p string, n int) string {
	t.Helper()
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b := make([]byte, n)
	if _, err := io.ReadFull(f, b); err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func pullLayout(t *testing.T, s *Store, imgs map[string]v1.Image, tag string) *Template {
	t.Helper()
	src := filepath.Join(t.TempDir(), "layout")
	writeLayout(t, src, imgs)
	tmpl, err := s.Pull(context.Background(), "oci-layout:"+src+":"+tag, nil)
	if err != nil {
		t.Fatal(err)
	}
	return tmpl
}

// TestEnsureDisk checks that EnsureDisk builds a sparse, read-only base disk
// once, with the layers in order, and that the store records it.
func TestEnsureDisk(t *testing.T) {
	s, u, dir := openStore(t)
	ctx := context.Background()
	img := testImage(t, runtime.GOARCH, nil,
		map[string]string{"etc/": "", "etc/os-release": "test"},
		map[string]string{"bin/": "", "bin/tool": strings.Repeat("t", 5000)})
	t0 := pullLayout(t, s, map[string]v1.Image{"v1": img}, "v1")
	if t0.BaseDisk != "" || t0.BaseDiskBytes != 0 {
		t.Fatalf("a pull made a base disk: %+v", t0)
	}
	if got := diskFiles(t, dir); len(got) != 0 {
		t.Fatalf("a pull wrote to the disk folder: %q", got)
	}
	before := s.Usage()

	b := &fakeBuilder{}
	var lines []string
	t1, err := s.EnsureDisk(ctx, t0.ID, b, func(l string) { lines = append(lines, l) })
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dir, "disks", hexOf(t0.Digest)+".ext4")
	if t1.BaseDisk != want {
		t.Errorf("base disk = %q, want %q", t1.BaseDisk, want)
	}
	if t1.RootfsDir != t0.RootfsDir || !isDir(t1.RootfsDir) {
		t.Errorf("the root file system changed: %q", t1.RootfsDir)
	}
	fi, err := os.Lstat(want)
	if err != nil {
		t.Fatal(err)
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o444 {
		t.Errorf("mode = %v, want a regular file with 0444", fi.Mode())
	}
	if size := wantDiskSize(t, img); fi.Size() != size {
		t.Errorf("disk length = %d, want %d", fi.Size(), size)
	}
	if t1.BaseDiskBytes <= 0 || t1.BaseDiskBytes != fileBytes(want) || t1.BaseDiskBytes > fi.Size()/100 {
		t.Errorf("base disk bytes = %d (length %d); want the few allocated blocks of a sparse file", t1.BaseDiskBytes, fi.Size())
	}
	if got := readHead(t, want, len(diskMarker)); got != diskMarker {
		t.Errorf("the disk starts with %q, not with what the builder wrote", got)
	}
	if got := diskFiles(t, dir); len(got) != 1 {
		t.Errorf("disk folder = %q, want only the disk", got)
	}
	if !strings.Contains(strings.Join(lines, "\n"), "building the base disk (2 layers") {
		t.Errorf("progress = %q", lines)
	}

	// The builder gets the layer blobs of the store, in order.
	mf, _ := img.Manifest()
	if len(b.layers) != 1 || len(b.layers[0]) != len(mf.Layers) {
		t.Fatalf("builder layers = %+v", b.layers)
	}
	for i, l := range b.layers[0] {
		d := mf.Layers[i]
		if l.Digest != d.Digest.String() || l.MediaType != string(d.MediaType) || l.Size != d.Size {
			t.Errorf("layer %d = %+v, want %+v", i, l, d)
		}
		if l.Path != filepath.Join(dir, "layout", "blobs", "sha256", d.Digest.Hex) {
			t.Errorf("layer %d path = %q", i, l.Path)
		}
	}
	if u.calls.Load() != 2 {
		t.Errorf("unpack calls = %d; EnsureDisk must not unpack", u.calls.Load())
	}

	// A second call finds the disk.
	t2, err := s.EnsureDisk(ctx, t0.Digest, b, nil)
	if err != nil || t2.BaseDisk != want || b.count() != 1 {
		t.Errorf("second EnsureDisk = %+v, %v; builds %d", t2, err, b.count())
	}
	if got, _ := s.Get(t0.ID); got.BaseDisk != want || got.BaseDiskBytes != t1.BaseDiskBytes {
		t.Errorf("Get = %+v", got)
	}
	if got := s.List(); len(got) != 1 || got[0].BaseDisk != want {
		t.Errorf("List = %+v", got)
	}
	if after := s.Usage(); after != before+t1.BaseDiskBytes {
		t.Errorf("usage = %d, want %d + %d", after, before, t1.BaseDiskBytes)
	}

	// The store opens again with the disk.
	s2, err := Open(dir, u)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s2.Get(t0.ID); err != nil || got.BaseDisk != want || got.BaseDiskBytes != t1.BaseDiskBytes || got.RootfsDir != t0.RootfsDir {
		t.Errorf("reopened Get = %+v, %v", got, err)
	}

	// Errors.
	if _, err := s.EnsureDisk(ctx, t0.ID, nil, nil); err == nil {
		t.Error("EnsureDisk with no builder: no error")
	}
	if _, err := s.EnsureDisk(ctx, "nope", b, nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("EnsureDisk of an unknown template: %v", err)
	}
}

// TestEnsureDiskShared checks that concurrent calls share one build, that
// a caller that leaves does not stop the build of the others, and that the
// build stops when all callers leave.
func TestEnsureDiskShared(t *testing.T) {
	s, _, dir := openStore(t)
	ctx := context.Background()
	a := pullLayout(t, s, map[string]v1.Image{"a": testImage(t, runtime.GOARCH, nil, map[string]string{"a": "1"})}, "a")

	b := &fakeBuilder{started: make(chan struct{}, 16), block: make(chan struct{})}
	var wg sync.WaitGroup
	errs := make(chan error, 6)
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := s.EnsureDisk(ctx, a.ID, b, nil)
			if err == nil && got.BaseDisk == "" {
				err = errors.New("no base disk")
			}
			errs <- err
		}()
	}
	<-b.started
	waittest.Blocked(t, 5, "templates.(*store).ensureDisk")
	// A caller that leaves does not stop the build.
	cctx, cancel := context.WithCancel(ctx)
	go func() {
		_, err := s.EnsureDisk(cctx, a.ID, b, nil)
		errs <- err
	}()
	waittest.Blocked(t, 6, "templates.(*store).ensureDisk")
	cancel()
	if err := <-errs; !errors.Is(err, context.Canceled) {
		t.Fatalf("the canceled caller got %v", err)
	}
	close(b.block)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	if b.count() != 1 {
		t.Errorf("builds = %d, want 1", b.count())
	}

	// When all callers leave, the build stops and leaves no file.
	c := pullLayout(t, s, map[string]v1.Image{"c": testImage(t, runtime.GOARCH, nil, map[string]string{"c": "1"})}, "c")
	b2 := &fakeBuilder{started: make(chan struct{}, 16), block: make(chan struct{})}
	cctx, cancel = context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		_, err := s.EnsureDisk(cctx, c.ID, b2, nil)
		done <- err
	}()
	<-b2.started
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("EnsureDisk = %v, want context.Canceled", err)
	}
	waitFor(t, func() bool {
		s.impl.mu.Lock()
		defer s.impl.mu.Unlock()
		return s.impl.leases[c.Digest] == 0 && s.impl.diskCalls[c.Digest] == nil
	})
	if got := diskFiles(t, dir); len(got) != 1 || got[0] != hexOf(a.Digest)+".ext4" {
		t.Errorf("disk folder = %q, want only the disk of a", got)
	}
	if got, _ := s.Get(c.ID); got.BaseDisk != "" {
		t.Errorf("a stopped build gave a disk: %+v", got)
	}
	// A new call builds again.
	b3 := &fakeBuilder{}
	if got, err := s.EnsureDisk(ctx, c.ID, b3, nil); err != nil || got.BaseDisk == "" || b3.count() != 1 {
		t.Errorf("EnsureDisk after a stop = %+v, %v", got, err)
	}
}

// TestEnsureDiskFailure checks that a failed build leaves no disk and no
// temporary file: the store renames only a complete disk into place.
func TestEnsureDiskFailure(t *testing.T) {
	s, _, dir := openStore(t)
	ctx := context.Background()
	tp := pullLayout(t, s, map[string]v1.Image{"x": testImage(t, runtime.GOARCH, nil, map[string]string{"x": "1"})}, "x")
	final := filepath.Join(dir, "disks", hexOf(tp.Digest)+".ext4")

	errBuild := errors.New("the builder VM stopped")
	tests := []struct {
		name  string
		after func(dst string) error
		want  string
	}{
		{"error", func(string) error { return errBuild }, "build the base disk: the builder VM stopped"},
		{"size", func(dst string) error { return os.Truncate(dst, 1<<20) }, "changed the size"},
		{"replaced", func(dst string) error {
			other := dst + ".other"
			if err := os.WriteFile(other, []byte("x"), 0o600); err != nil {
				return err
			}
			return os.Rename(other, dst)
		}, "replaced the base disk file"},
		{"link", func(dst string) error {
			if err := os.Remove(dst); err != nil {
				return err
			}
			return os.Symlink("/etc/passwd", dst)
		}, "replaced the base disk file"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b := &fakeBuilder{after: tc.after}
			_, err := s.EnsureDisk(ctx, tp.ID, b, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("EnsureDisk = %v, want %q", err, tc.want)
			}
			if tc.name == "error" && !errors.Is(err, errBuild) {
				t.Errorf("the error does not wrap the builder error: %v", err)
			}
			if _, err := os.Lstat(final); !os.IsNotExist(err) {
				t.Errorf("a failed build left the disk: %v", err)
			}
			if got := diskFiles(t, dir); len(got) != 0 {
				t.Errorf("a failed build left files: %q", got)
			}
			if got, _ := s.Get(tp.ID); got.BaseDisk != "" || got.BaseDiskBytes != 0 {
				t.Errorf("a failed build is recorded: %+v", got)
			}
		})
	}
	// A good build after the failures.
	if got, err := s.EnsureDisk(ctx, tp.ID, &fakeBuilder{}, nil); err != nil || got.BaseDisk != final {
		t.Fatalf("EnsureDisk = %+v, %v", got, err)
	}
}

// TestDiskCrashLeftovers checks that Open removes unfinished disks and
// disks of unknown templates, and keeps the disks of its templates and
// files that the store did not make.
func TestDiskCrashLeftovers(t *testing.T) {
	s, u, dir := openStore(t)
	tp := pullLayout(t, s, map[string]v1.Image{"x": testImage(t, runtime.GOARCH, nil, map[string]string{"x": "1"})}, "x")
	if _, err := s.EnsureDisk(context.Background(), tp.ID, &fakeBuilder{}, nil); err != nil {
		t.Fatal(err)
	}
	disks := filepath.Join(dir, "disks")
	other := strings.Repeat("e", 64)
	stale := []string{
		hexOf(tp.Digest) + ".ext4.tmp-123", // an unfinished build of a template
		other + ".ext4.tmp-456",            // an unfinished build of an unknown digest
		other + ".ext4",                    // a disk of a removed template
	}
	for _, n := range stale {
		if err := os.WriteFile(filepath.Join(disks, n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(disks, "notes.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, u); err != nil {
		t.Fatal(err)
	}
	got := diskFiles(t, dir)
	slices.Sort(got)
	if want := []string{hexOf(tp.Digest) + ".ext4", "notes.txt"}; !slices.Equal(got, want) {
		t.Errorf("disk folder = %q, want %q", got, want)
	}
}

// TestLazyRootfs checks that a template can have a base disk and no root
// file system, that the store keeps it, and that EnsureRootfs and Pull add
// the root file system later.
func TestLazyRootfs(t *testing.T) {
	s, u, dir := openStore(t)
	ctx := context.Background()
	img := testImage(t, runtime.GOARCH, nil,
		map[string]string{"etc/": "", "etc/os-release": "lazy"},
		map[string]string{"bin/": "", "bin/tool": "t"})
	src := filepath.Join(t.TempDir(), "layout")
	writeLayout(t, src, map[string]v1.Image{"v1": img})
	ref := "oci-layout:" + src + ":v1"

	if _, err := s.PullWith(ctx, ref, PullOptions{NoRootfs: true}, nil); err == nil {
		t.Error("a pull with no artefact: no error")
	}

	b := &fakeBuilder{}
	tmpl, err := s.PullWith(ctx, ref, PullOptions{NoRootfs: true, Disk: b}, nil)
	if err != nil {
		t.Fatal(err)
	}
	rootfs := filepath.Join(dir, "rootfs", hexOf(tmpl.Digest))
	if tmpl.RootfsDir != "" || tmpl.SizeBytes != 0 || isDir(rootfs) {
		t.Errorf("a pull with NoRootfs unpacked: %+v", tmpl)
	}
	if tmpl.BaseDisk == "" || tmpl.Ref != ref || b.count() != 1 {
		t.Errorf("template = %+v, builds %d", tmpl, b.count())
	}
	if u.calls.Load() != 0 {
		t.Errorf("unpack calls = %d, want 0", u.calls.Load())
	}
	if again, err := s.PullWith(ctx, ref, PullOptions{NoRootfs: true, Disk: b}, nil); err != nil || again.BaseDisk != tmpl.BaseDisk || b.count() != 1 {
		t.Errorf("second pull = %+v, %v; builds %d", again, err, b.count())
	}

	// The store keeps a template with only a base disk.
	s2, err := Open(dir, u)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s2.Get(ref)
	if err != nil || got.BaseDisk != tmpl.BaseDisk || got.RootfsDir != "" {
		t.Fatalf("reopened Get = %+v, %v", got, err)
	}

	// EnsureRootfs unpacks the blobs of the store once.
	var lines []string
	withRoot, err := s2.EnsureRootfs(ctx, ref, func(l string) { lines = append(lines, l) })
	if err != nil {
		t.Fatal(err)
	}
	if withRoot.RootfsDir != rootfs || withRoot.SizeBytes <= 0 || withRoot.BaseDisk != tmpl.BaseDisk {
		t.Errorf("EnsureRootfs = %+v", withRoot)
	}
	if got := readFile(t, filepath.Join(rootfs, "etc/os-release")); got != "lazy" {
		t.Errorf("os-release = %q", got)
	}
	if u.calls.Load() != 2 || !slices.Contains(lines, "unpacking 2 layers") {
		t.Errorf("unpack calls = %d, progress %q", u.calls.Load(), lines)
	}
	if _, err := s2.EnsureRootfs(ctx, withRoot.ID, nil); err != nil || u.calls.Load() != 2 {
		t.Errorf("second EnsureRootfs: %v, unpack calls %d", err, u.calls.Load())
	}
	if _, err := s2.EnsureRootfs(ctx, "nope", nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("EnsureRootfs of an unknown template: %v", err)
	}
	// Pull finds both artefacts.
	if got, err := s2.Pull(ctx, ref, nil); err != nil || got.RootfsDir != rootfs || got.BaseDisk != tmpl.BaseDisk || u.calls.Load() != 2 {
		t.Errorf("Pull = %+v, %v; unpack calls %d", got, err, u.calls.Load())
	}
}

// TestPullAddsRootfs checks that Pull unpacks a template that has only a
// base disk, and keeps its references and its disk.
func TestPullAddsRootfs(t *testing.T) {
	s, u, _ := openStore(t)
	ctx := context.Background()
	img := testImage(t, runtime.GOARCH, nil, map[string]string{"f": "1"})
	src1 := filepath.Join(t.TempDir(), "layout")
	src2 := filepath.Join(t.TempDir(), "layout")
	writeLayout(t, src1, map[string]v1.Image{"one": img})
	writeLayout(t, src2, map[string]v1.Image{"two": img})
	ref1, ref2 := "oci-layout:"+src1+":one", "oci-layout:"+src2+":two"

	diskOnly, err := s.PullWith(ctx, ref1, PullOptions{NoRootfs: true, Disk: &fakeBuilder{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	both, err := s.Pull(ctx, ref2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if both.Digest != diskOnly.Digest || !isDir(both.RootfsDir) || both.BaseDisk != diskOnly.BaseDisk {
		t.Errorf("Pull = %+v", both)
	}
	if !slices.Equal(both.Refs, []string{ref1, ref2}) || u.calls.Load() != 1 {
		t.Errorf("refs = %q, unpack calls %d", both.Refs, u.calls.Load())
	}

	// A pull with a root file system and a disk makes both for a new
	// template.
	img2 := testImage(t, runtime.GOARCH, nil, map[string]string{"g": "2"})
	src3 := filepath.Join(t.TempDir(), "layout")
	writeLayout(t, src3, map[string]v1.Image{"three": img2})
	b := &fakeBuilder{}
	t3, err := s.PullWith(ctx, "oci-layout:"+src3+":three", PullOptions{Disk: b}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !isDir(t3.RootfsDir) || !isDiskFile(t3.BaseDisk) || b.count() != 1 {
		t.Errorf("PullWith(Disk) = %+v, builds %d", t3, b.count())
	}
	// A failed disk build of a pull with no root file system records no
	// template.
	img3 := testImage(t, runtime.GOARCH, nil, map[string]string{"h": "3"})
	src4 := filepath.Join(t.TempDir(), "layout")
	writeLayout(t, src4, map[string]v1.Image{"four": img3})
	bad := &fakeBuilder{after: func(string) error { return errors.New("no space") }}
	if _, err := s.PullWith(ctx, "oci-layout:"+src4+":four", PullOptions{NoRootfs: true, Disk: bad}, nil); err == nil {
		t.Fatal("a failed disk build: no error")
	}
	if _, err := s.Get(digestOf(t, img3)); !errors.Is(err, ErrNotFound) {
		t.Errorf("a template with no artefact is recorded: %v", err)
	}

	// A pull with a disk builder finds a template with both artefacts. It
	// adds the disk to a template that has only a root file system, and
	// does not unpack again.
	b4 := &fakeBuilder{}
	t4, err := s.PullWith(ctx, ref2, PullOptions{NoRootfs: true, Disk: b4}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if t4.Digest != both.Digest || t4.RootfsDir != both.RootfsDir || t4.BaseDisk != both.BaseDisk || b4.count() != 0 {
		t.Errorf("PullWith of a template with both artefacts = %+v, builds %d", t4, b4.count())
	}
	img5 := testImage(t, runtime.GOARCH, nil, map[string]string{"i": "5"})
	src5 := filepath.Join(t.TempDir(), "layout")
	writeLayout(t, src5, map[string]v1.Image{"five": img5})
	ref5 := "oci-layout:" + src5 + ":five"
	t5, err := s.Pull(ctx, ref5, nil)
	if err != nil {
		t.Fatal(err)
	}
	calls := u.calls.Load()
	t5d, err := s.PullWith(ctx, ref5, PullOptions{NoRootfs: true, Disk: b4}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if t5d.RootfsDir != t5.RootfsDir || !isDiskFile(t5d.BaseDisk) || b4.count() != 1 || u.calls.Load() != calls {
		t.Errorf("PullWith = %+v, builds %d, unpack calls %d", t5d, b4.count(), u.calls.Load()-calls)
	}
}

// TestPullWithDiskEdges checks that a pull with a disk builder makes the
// disk again when the disk file of the record is gone, and that a failed
// disk build of a pull still drops the template that the moved reference
// left with no reference.
func TestPullWithDiskEdges(t *testing.T) {
	s, _, _ := openStore(t)
	ctx := context.Background()
	s.SetInUse(func(string) bool { return false })

	// A disk-only template whose disk file is gone.
	img := testImage(t, runtime.GOARCH, nil, map[string]string{"f": "1"})
	src := filepath.Join(t.TempDir(), "layout")
	writeLayout(t, src, map[string]v1.Image{"one": img})
	ref := "oci-layout:" + src + ":one"
	diskOnly, err := s.PullWith(ctx, ref, PullOptions{NoRootfs: true, Disk: &fakeBuilder{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(diskOnly.BaseDisk); err != nil {
		t.Fatal(err)
	}
	b := &fakeBuilder{}
	both, err := s.PullWith(ctx, ref, PullOptions{Disk: b}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !isDir(both.RootfsDir) || !isDiskFile(both.BaseDisk) || b.count() != 1 {
		t.Errorf("PullWith = %+v, builds %d; want both artefacts and a new disk", both, b.count())
	}

	// The tag moves to a template that the store has, and the disk build
	// fails. The old template has no reference and no sandbox uses it.
	imgNew := testImage(t, runtime.GOARCH, nil, map[string]string{"f": "2"})
	src2 := filepath.Join(t.TempDir(), "layout")
	writeLayout(t, src2, map[string]v1.Image{"cur": img})
	cur := "oci-layout:" + src2 + ":cur"
	if _, err := s.Pull(ctx, cur, nil); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "layout")
	writeLayout(t, other, map[string]v1.Image{"new": imgNew})
	newT, err := s.Pull(ctx, "oci-layout:"+other+":new", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Remove(ref, nil); err != nil {
		t.Fatal(err)
	}
	writeLayout(t, src2, map[string]v1.Image{"cur": imgNew})
	bad := &fakeBuilder{after: func(string) error { return errors.New("no space") }}
	if _, err := s.PullWith(ctx, cur, PullOptions{NoRootfs: true, Disk: bad}, nil); err == nil {
		t.Fatal("a failed disk build: no error")
	}
	if got, err := s.Get(cur); err != nil || got.Digest != newT.Digest {
		t.Errorf("Get(%s) = %+v, %v; want the new template", cur, got, err)
	}
	if _, err := s.Get(both.Digest); !errors.Is(err, ErrNotFound) {
		t.Errorf("the template with no reference stays after the failed pull: %v", err)
	}
}

// TestDiskRemoveAndGC checks that Remove, GC and PruneDangling remove both
// artefacts of a template.
func TestDiskRemoveAndGC(t *testing.T) {
	s, _, dir := openStore(t)
	ctx := context.Background()
	src := filepath.Join(t.TempDir(), "layout")
	imgA := testImage(t, runtime.GOARCH, nil, map[string]string{"a": "1"})
	imgB := testImage(t, runtime.GOARCH, nil, map[string]string{"b": "2"})
	imgC := testImage(t, runtime.GOARCH, nil, map[string]string{"c": "3"})
	imgC2 := testImage(t, runtime.GOARCH, nil, map[string]string{"c": "4"})
	writeLayout(t, src, map[string]v1.Image{"a": imgA, "b": imgB, "c": imgC})
	b := &fakeBuilder{}
	ta, err := s.PullWith(ctx, "oci-layout:"+src+":a", PullOptions{Disk: b}, nil)
	if err != nil {
		t.Fatal(err)
	}
	tb, err := s.PullWith(ctx, "oci-layout:"+src+":b", PullOptions{NoRootfs: true, Disk: b}, nil)
	if err != nil {
		t.Fatal(err)
	}
	tc, err := s.PullWith(ctx, "oci-layout:"+src+":c", PullOptions{NoRootfs: true, Disk: b}, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Remove.
	if err := s.Remove(tb.ID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(tb.BaseDisk); !os.IsNotExist(err) {
		t.Errorf("Remove left the disk: %v", err)
	}

	// PruneDangling: the tag of c moves while a sandbox uses c.
	used := map[string]bool{tc.Digest: true}
	var mu sync.Mutex
	inUse := func(d string) bool {
		mu.Lock()
		defer mu.Unlock()
		return used[d]
	}
	s.SetInUse(inUse)
	writeLayout(t, src, map[string]v1.Image{"a": imgA, "c": imgC2})
	if _, err := s.Pull(ctx, "oci-layout:"+src+":c", nil); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get(tc.ID); err != nil || len(got.Refs) != 0 || got.BaseDisk == "" {
		t.Fatalf("dangling template = %+v, %v", got, err)
	}
	mu.Lock()
	delete(used, tc.Digest)
	mu.Unlock()
	freed, err := s.PruneDangling(inUse)
	if err != nil {
		t.Fatal(err)
	}
	if freed < tc.BaseDiskBytes {
		t.Errorf("PruneDangling freed %d, want at least the disk (%d)", freed, tc.BaseDiskBytes)
	}
	if _, err := os.Lstat(tc.BaseDisk); !os.IsNotExist(err) {
		t.Errorf("PruneDangling left the disk: %v", err)
	}

	// GC keeps a used template, then removes both artefacts.
	if _, err := s.GC(func(d string) bool { return d == ta.Digest }); err != nil {
		t.Fatal(err)
	}
	if !isDiskFile(ta.BaseDisk) || !isDir(ta.RootfsDir) {
		t.Fatal("GC removed the artefacts of a used template")
	}
	freed, err = s.GC(nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := ta.SizeBytes + ta.BaseDiskBytes; freed < want {
		t.Errorf("GC freed %d, want at least %d", freed, want)
	}
	if len(s.List()) != 0 {
		t.Errorf("templates after GC: %+v", s.List())
	}
	if got := diskFiles(t, dir); len(got) != 0 {
		t.Errorf("disk folder after GC = %q", got)
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, "rootfs")); len(entries) != 0 {
		t.Errorf("%d root file systems stay", len(entries))
	}
}

// TestDiskLease checks that a running disk build holds its template:
// Remove gives ErrInUse, and GC and PruneDangling keep the template and the
// unfinished disk.
func TestDiskLease(t *testing.T) {
	s, _, dir := openStore(t)
	ctx := context.Background()
	src := filepath.Join(t.TempDir(), "layout")
	img := testImage(t, runtime.GOARCH, nil, map[string]string{"v": "1"})
	writeLayout(t, src, map[string]v1.Image{"cur": img})
	tp, err := s.Pull(ctx, "oci-layout:"+src+":cur", nil)
	if err != nil {
		t.Fatal(err)
	}
	none := func(string) bool { return false }

	b := &fakeBuilder{started: make(chan struct{}, 1), block: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		_, err := s.EnsureDisk(ctx, tp.ID, b, nil)
		done <- err
	}()
	<-b.started
	if err := s.Remove(tp.ID, none); !errors.Is(err, ErrInUse) {
		t.Fatalf("Remove during a disk build = %v, want ErrInUse", err)
	}
	if _, err := s.GC(none); err != nil {
		t.Fatal(err)
	}
	// The tag moves: the template has no reference.
	writeLayout(t, src, map[string]v1.Image{"cur": testImage(t, runtime.GOARCH, nil, map[string]string{"v": "2"})})
	if _, err := s.Pull(ctx, "oci-layout:"+src+":cur", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PruneDangling(none); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(tp.ID); err != nil {
		t.Fatalf("a removal took the template of a disk build: %v", err)
	}
	if got := diskFiles(t, dir); len(got) != 1 || !strings.HasPrefix(got[0], hexOf(tp.Digest)+".ext4.tmp-") {
		t.Fatalf("disk folder during the build = %q", got)
	}

	close(b.block)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(tp.ID)
	if err != nil || !isDiskFile(got.BaseDisk) {
		t.Fatalf("after the build: %+v, %v", got, err)
	}
	waitFor(t, func() bool {
		s.impl.mu.Lock()
		defer s.impl.mu.Unlock()
		return s.impl.leases[tp.Digest] == 0
	})
	if _, err := s.PruneDangling(none); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(tp.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("after the build, PruneDangling keeps the template: %v", err)
	}
	if _, err := os.Lstat(got.BaseDisk); !os.IsNotExist(err) {
		t.Errorf("PruneDangling left the disk: %v", err)
	}
}

// TestEnsureDiskWaitsForRemoval checks that EnsureDisk waits for a removal
// that checks the template, and then does not find it.
func TestEnsureDiskWaitsForRemoval(t *testing.T) {
	s, _, dir := openStore(t)
	ctx := context.Background()
	tp := pullLayout(t, s, map[string]v1.Image{"x": testImage(t, runtime.GOARCH, nil, map[string]string{"x": "1"})}, "x")
	b := &fakeBuilder{}
	got := make(chan error, 1)
	checking := func(d string) bool {
		go func() {
			_, err := s.EnsureDisk(ctx, d, b, nil)
			got <- err
		}()
		select {
		case err := <-got:
			t.Errorf("EnsureDisk did not wait for the removal: %v", err)
		case <-time.After(100 * time.Millisecond):
		}
		return false
	}
	if err := s.Remove(tp.ID, checking); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-got:
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("EnsureDisk after the removal: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("EnsureDisk still waits")
	}
	if b.count() != 0 || len(diskFiles(t, dir)) != 0 {
		t.Errorf("builds %d, disk folder %q", b.count(), diskFiles(t, dir))
	}
}

func TestDiskSize(t *testing.T) {
	const gib, mib = int64(1) << 30, int64(1) << 20
	tests := []struct {
		sizes []int64
		want  int64
	}{
		{nil, 2 * gib},
		{[]int64{1}, 2*gib + mib},
		{[]int64{mib}, 2*gib + 4*mib},
		{[]int64{mib / 2, mib / 2}, 2*gib + 4*mib},
		{[]int64{100 * mib, 1}, 2*gib + 401*mib},
		{[]int64{10 * gib}, 42 * gib},
	}
	for _, tc := range tests {
		var layers []Layer
		for _, n := range tc.sizes {
			layers = append(layers, Layer{Size: n})
		}
		got, err := diskSize(layers)
		if err != nil || got != tc.want {
			t.Errorf("diskSize(%v) = %d, %v; want %d", tc.sizes, got, err, tc.want)
		}
	}
	for _, bad := range [][]int64{{-1}, {maxDiskBytes}, {maxDiskBytes / 4}, {1 << 62, 1 << 62}} {
		var layers []Layer
		for _, n := range bad {
			layers = append(layers, Layer{Size: n})
		}
		if got, err := diskSize(layers); err == nil {
			t.Errorf("diskSize(%v) = %d, no error", bad, got)
		}
	}
}

func TestParseDiskName(t *testing.T) {
	h := strings.Repeat("a", 64)
	tests := []struct {
		name string
		disk string
		kind diskKind
	}{
		{h + ".ext4", h + ".ext4", diskFinal},
		{h + ".ext4.tmp-123", h + ".ext4", diskTmp},
		{h + ".ext4.trash-12ab", h + ".ext4", diskTrash},
		{strings.Repeat("b", 128) + ".ext4", strings.Repeat("b", 128) + ".ext4", diskFinal},
		{h + ".ext4.tmp-", "", diskNone},
		{h + ".ext4.trash-", "", diskNone},
		{h + ".ext4x", "", diskNone},
		{h + ".img", "", diskNone},
		{h, "", diskNone},
		{strings.Repeat("A", 64) + ".ext4", "", diskNone},
		{strings.Repeat("a", 63) + ".ext4", "", diskNone},
		{"../" + h + ".ext4", "", diskNone},
		{"notes.txt", "", diskNone},
	}
	for _, tc := range tests {
		disk, kind := parseDiskName(tc.name)
		if disk != tc.disk || kind != tc.kind {
			t.Errorf("parseDiskName(%q) = %q, %v", tc.name, disk, kind)
		}
	}
}
