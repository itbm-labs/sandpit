package templates

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"
)

// splitBuilder is a LayersDiskBuilder for the tests. It writes the digests
// of the layers of a disk into the file. In a layers disk, they follow a
// hash of the text of the base disk, so that a test can see what a sandbox
// gets.
type splitBuilder struct {
	mu sync.Mutex
	// builds has a line for each build: "base" or "layers" with the number
	// of the layers.
	builds []string
	// layersErr is the error of BuildLayersDisk.
	layersErr error
	// before runs at the start of each build.
	before func(ctx context.Context, what string) error
}

func (b *splitBuilder) build(ctx context.Context, what string, layers []Layer, below, dst string) error {
	what = fmt.Sprintf("%s %d", what, len(layers))
	b.mu.Lock()
	b.builds = append(b.builds, what)
	b.mu.Unlock()
	if b.before != nil {
		if err := b.before(ctx, what); err != nil {
			return err
		}
	}
	text := below
	for _, l := range layers {
		text += l.Digest + "\n"
	}
	f, err := os.OpenFile(dst, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	if _, err := f.WriteAt([]byte(text+"end"), 0); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func (b *splitBuilder) BuildDisk(ctx context.Context, layers []Layer, dst string) error {
	return b.build(ctx, "base", layers, "", dst)
}

func (b *splitBuilder) BuildLayersDisk(ctx context.Context, base string, layers []Layer, dst string) error {
	fi, err := os.Lstat(base)
	if err != nil || fi.Mode().Perm()&0o222 != 0 {
		return fmt.Errorf("the base disk: %v, %v", fi, err)
	}
	if b.layersErr != nil {
		b.mu.Lock()
		b.builds = append(b.builds, "failed layers")
		b.mu.Unlock()
		return b.layersErr
	}
	text, err := builderText(base)
	if err != nil {
		return err
	}
	return b.build(ctx, "layers", layers, above(text)+"\n", dst)
}

// take returns the builds since the last call.
func (b *splitBuilder) take() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := strings.Join(b.builds, ", ")
	b.builds = nil
	return out
}

// builderText returns the lines that splitBuilder wrote into a disk.
func builderText(p string) ([]string, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b := make([]byte, 64<<10)
	if _, err := io.ReadFull(f, b); err != nil {
		return nil, err
	}
	text, _, ok := strings.Cut(string(b), "end")
	if !ok {
		return nil, fmt.Errorf("%s has no text of the builder", p)
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n"), nil
}

// above is the first line of a layers disk on a base disk with the text
// base.
func above(base []string) string { return "above " + layersID(nil, base) }

// checkDisks checks that the disks of tm have all its layers, one time.
func checkDisks(t *testing.T, tm *Template, img v1.Image) {
	t.Helper()
	if tm.BaseDisk == "" || !tm.hasDisk(false) {
		t.Fatalf("template %s has the disks %q and %q", tm.ID, tm.BaseDisk, tm.LayersDisk)
	}
	got, err := builderText(tm.BaseDisk)
	if err != nil {
		t.Fatal(err)
	}
	size := fileBytes(tm.BaseDisk)
	if tm.LayersDisk != "" {
		top, err := builderText(tm.LayersDisk)
		if err != nil {
			t.Fatal(err)
		}
		if top[0] != above(got) {
			t.Errorf("the layers disk of %s is %q, but the base disk has %q", tm.ID, top[0], got)
		}
		got = append(got, top[1:]...)
		size += fileBytes(tm.LayersDisk)
	}
	if want := descDigests(mustManifest(t, img).Layers); !slices.Equal(got, want) {
		t.Errorf("the disks of %s have the layers %q, want %q", tm.ID, got, want)
	}
	if tm.LayersDisk == "" && tm.BaseDiskBytes < size || tm.LayersDisk != "" && tm.BaseDiskBytes != size {
		t.Errorf("template %s: %d disk bytes, the files have %d", tm.ID, tm.BaseDiskBytes, size)
	}
}

// noHolds checks that no build left a hold of a disk or an unfinished or
// removed disk.
func noHolds(t *testing.T, s *Store, dir string) {
	t.Helper()
	s.impl.mu.Lock()
	holds := len(s.impl.diskHolds)
	s.impl.mu.Unlock()
	if holds != 0 {
		t.Errorf("%d disks are held", holds)
	}
	for _, n := range diskFiles(t, dir) {
		if _, kind := parseDiskName(n); kind == diskTmp || kind == diskTrash {
			t.Errorf("the file %s is still there", n)
		}
	}
}

// diskStore returns a store that shares base disks of each size, and a
// function that pulls an image with only its disks.
func diskStore(t *testing.T) (s *Store, dir string, imgs map[string]v1.Image, pull func(name string, b DiskBuilder) *Template) {
	t.Helper()
	s, _, dir = openStackStore(t)
	s.impl.minShared = 0
	imgs = layerImages(t)
	src := filepath.Join(t.TempDir(), "layout")
	writeLayout(t, src, imgs)
	return s, dir, imgs, func(name string, b DiskBuilder) *Template {
		t.Helper()
		tm, err := s.PullWith(t.Context(), "oci-layout:"+src+":"+name, PullOptions{NoRootfs: true, Disk: b}, nil)
		if err != nil {
			t.Fatal(err)
		}
		checkDisks(t, tm, imgs[name])
		return tm
	}
}

// TestSharedBaseDisk checks that the templates on one base image share its
// disk, that a removal keeps a disk that another template has, and that a
// new start of the daemon finds the same disks.
func TestSharedBaseDisk(t *testing.T) {
	s, dir, imgs, pull := diskStore(t)
	b := &splitBuilder{}
	base := pull("base", b)
	if got := b.take(); got != "base 3" || base.LayersDisk != "" {
		t.Errorf("base: builds %q, layers disk %q", got, base.LayersDisk)
	}
	alpha, beta := pull("alpha", b), pull("beta", b)
	if got := b.take(); got != "layers 1, layers 1" || alpha.BaseDisk != base.BaseDisk || beta.BaseDisk != base.BaseDisk {
		t.Errorf("alpha and beta: builds %q, base disks %q and %q", got, alpha.BaseDisk, beta.BaseDisk)
	}
	gamma := pull("gamma", b)
	if got := b.take(); got != "layers 2" || gamma.BaseDisk != base.BaseDisk {
		t.Errorf("gamma: builds %q, base disk %q", got, gamma.BaseDisk)
	}
	if got := diskFiles(t, dir); len(got) != 4 {
		t.Errorf("disks %q", got)
	}
	// The usage counts the shared disk one time.
	var want int64
	for _, n := range diskFiles(t, dir) {
		want += fileBytes(filepath.Join(dir, "disks", n))
	}
	if got := s.Usage(); got != want+layoutBytes(t, dir) {
		t.Errorf("usage %d, want %d", got, want+layoutBytes(t, dir))
	}

	// The base image goes, and its disk stays for the others, also for a
	// new store.
	remove(t, s, base.ID)
	if _, err := s.GC(func(string) bool { return true }); err != nil {
		t.Fatal(err)
	}
	s = reopen(t, dir, &stackUnpacker{})
	for name, tm := range map[string]*Template{"alpha": alpha, "beta": beta, "gamma": gamma} {
		got, err := s.Get(tm.ID)
		if err != nil {
			t.Fatal(err)
		}
		checkDisks(t, got, imgs[name])
		if got.BaseDisk != tm.BaseDisk || got.LayersDisk != tm.LayersDisk || got.BaseDiskBytes != tm.BaseDiskBytes {
			t.Errorf("%s after a new start: %+v, before: %+v", name, got, tm)
		}
	}
	remove(t, s, alpha.ID)
	remove(t, s, gamma.ID)
	if got, _ := s.Get(beta.ID); got == nil || !got.hasDisk(false) {
		t.Errorf("beta after the other removals: %+v", got)
	}
	if got := diskFiles(t, dir); len(got) != 2 {
		t.Errorf("disks %q, want the two of beta", got)
	}
	remove(t, s, beta.ID)
	if got := diskFiles(t, dir); len(got) != 0 {
		t.Errorf("disks %q in an empty store", got)
	}
	noHolds(t, s, dir)
}

// TestSharedBaseDiskFromSibling checks a template that has its lowest layers
// in common with a template whose disk has all the layers: the store makes a
// base disk of the common layers, and the next template uses it.
func TestSharedBaseDiskFromSibling(t *testing.T) {
	s, dir, _, pull := diskStore(t)
	b := &splitBuilder{}
	pull("alpha", b)
	if got := b.take(); got != "base 4" {
		t.Errorf("alpha: builds %q", got)
	}
	beta := pull("beta", b)
	if got := b.take(); got != "base 3, layers 1" {
		t.Errorf("beta: builds %q", got)
	}
	// The base image has exactly the layers of the shared base disk.
	base := pull("base", b)
	if got := b.take(); got != "" || base.BaseDisk != beta.BaseDisk || base.LayersDisk != "" {
		t.Errorf("base: builds %q, disks %q and %q", got, base.BaseDisk, base.LayersDisk)
	}
	remove(t, s, beta.ID)
	if got, _ := s.Get(base.ID); !got.hasDisk(true) {
		t.Errorf("the removal of beta took the disk of the base image: %+v", got)
	}
	noHolds(t, s, dir)
}

// TestSharedBaseDiskMinimum checks that a small common part does not make a
// second disk.
func TestSharedBaseDiskMinimum(t *testing.T) {
	s, _, _, pull := diskStore(t)
	s.impl.minShared = minSharedBytes
	b := &splitBuilder{}
	pull("base", b)
	pull("alpha", b)
	pull("beta", b)
	if got := b.take(); got != "base 3, base 4, base 4" {
		t.Errorf("builds %q", got)
	}
}

// TestDeriveSharesBaseDisk checks that Derive puts the base image on a disk
// of its own, also when no template of the base image exists and the image is
// small, and that a saved template uses the same base disk.
func TestDeriveSharesBaseDisk(t *testing.T) {
	s, _, dir := openStackStore(t)
	reg := newDeriveRegistry(t)
	base := reg.host + "/lib/base:1"
	push(t, base, layerImages(t)["base"])
	b := &splitBuilder{}
	var first *Template
	for i, key := range []string{"one", "two"} {
		o, _ := agentLayer(t, base, "agents.sandpit.invalid/"+key+":1", key)
		o.Artefacts = PullOptions{NoRootfs: true, Disk: b}
		tm, err := s.Derive(t.Context(), o, nil)
		if err != nil {
			t.Fatal(err)
		}
		want := "base 3, layers 1"
		if i > 0 {
			want = "layers 1"
		}
		if got := b.take(); got != want || tm.LayersDisk == "" {
			t.Errorf("%s: builds %q, want %q; layers disk %q", key, got, want, tm.LayersDisk)
		}
		if first == nil {
			first = tm
		} else if tm.BaseDisk != first.BaseDisk {
			t.Errorf("the base disks %q and %q", first.BaseDisk, tm.BaseDisk)
		}
	}

	// EnsureDisk after a pull for the other backend makes the same split.
	o, _ := agentLayer(t, base, "agents.sandpit.invalid/three:1", "three")
	tm, err := s.Derive(t.Context(), o, nil)
	if err != nil {
		t.Fatal(err)
	}
	if tm, err = s.EnsureDisk(t.Context(), tm.ID, b, nil); err != nil {
		t.Fatal(err)
	}
	if got := b.take(); got != "layers 1" || tm.BaseDisk != first.BaseDisk || len(tm.Rootfs()) == 0 {
		t.Errorf("EnsureDisk: builds %q, %+v", got, tm)
	}
	noHolds(t, s, dir)
	checkIdle(t, s)
}

// TestOneDisk checks that a caller that needs one disk gets it, also when
// the template has two disks, and that both kinds stay usable.
func TestOneDisk(t *testing.T) {
	s, dir, imgs, pull := diskStore(t)
	b := &splitBuilder{}
	pull("base", b)
	alpha := pull("alpha", b)
	b.take()
	one, err := s.EnsureOneDisk(t.Context(), alpha.ID, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	checkDisks(t, one, imgs["alpha"])
	if got := b.take(); got != "base 4" || one.LayersDisk != "" || one.BaseDisk == alpha.BaseDisk {
		t.Errorf("EnsureOneDisk: builds %q, %+v", got, one)
	}
	// A running sandbox can use the two disks of before.
	if !isDiskFile(alpha.BaseDisk) || !isDiskFile(alpha.LayersDisk) {
		t.Error("EnsureOneDisk removed the other disks")
	}
	for range 2 {
		got, err := s.EnsureDisk(t.Context(), alpha.ID, b, nil)
		if err != nil || got.BaseDisk != one.BaseDisk || got.LayersDisk != "" || got.BaseDiskBytes != one.BaseDiskBytes {
			t.Errorf("EnsureDisk after it: %+v, %v", got, err)
		}
		s = reopen(t, dir, &stackUnpacker{})
	}
	if got := b.take(); got != "" {
		t.Errorf("more builds: %q", got)
	}

	// A builder that cannot make a layers disk always gets one disk.
	beta := pull("beta", &fakeDisk{b})
	if got := b.take(); got != "base 4" || beta.LayersDisk != "" {
		t.Errorf("beta: builds %q, %+v", got, beta)
	}
	remove(t, s, alpha.ID)
	if isDiskFile(alpha.LayersDisk) || isDiskFile(one.BaseDisk) {
		t.Error("the removal left disks of the template")
	}
}

// fakeDisk hides BuildLayersDisk of a builder.
type fakeDisk struct{ b *splitBuilder }

func (d *fakeDisk) BuildDisk(ctx context.Context, layers []Layer, dst string) error {
	return d.b.BuildDisk(ctx, layers, dst)
}

// TestSharedBaseDiskOldStore checks a store of an earlier version, which has
// only "<digest hex>.ext4" for each template and no disks in its index: the
// templates work as before, and the disk of the base image is the base disk
// of a new template, with no download.
func TestSharedBaseDiskOldStore(t *testing.T) {
	s, dir, imgs, pull := diskStore(t)
	b := &splitBuilder{}
	old := []*Template{pull("base", &fakeDisk{b}), pull("beta", &fakeDisk{b})}
	b.take()
	asOldIndex(t, dir)
	s2 := reopen(t, dir, &stackUnpacker{})
	*s = *s2
	s.impl.minShared = 0
	for i, name := range []string{"base", "beta"} {
		got, err := s.EnsureDisk(t.Context(), old[i].ID, b, nil)
		if err != nil {
			t.Fatal(err)
		}
		checkDisks(t, got, imgs[name])
		if got.BaseDisk != filepath.Join(dir, "disks", hexOf(got.Digest)+".ext4") || got.LayersDisk != "" {
			t.Errorf("%s: %+v", name, got)
		}
	}
	alpha := pull("alpha", b)
	if got := b.take(); got != "layers 1" || alpha.BaseDisk != old[0].BaseDisk {
		t.Errorf("alpha: builds %q, %+v", got, alpha)
	}
}

// TestLayersDiskFailure checks that a failed layers disk gives one disk
// with all the layers, and that a failed base disk and a cancelled build
// give an error. No build leaves a file.
func TestLayersDiskFailure(t *testing.T) {
	s, dir, imgs, pull := diskStore(t)
	b := &splitBuilder{layersErr: errors.New("no overlay in the guest")}
	pull("base", b)
	b.take()
	src := filepath.Join(t.TempDir(), "layout")
	writeLayout(t, src, imgs)
	var lines []string
	tm, err := s.PullWith(t.Context(), "oci-layout:"+src+":alpha", PullOptions{NoRootfs: true, Disk: b}, func(l string) { lines = append(lines, l) })
	if err != nil {
		t.Fatal(err)
	}
	checkDisks(t, tm, imgs["alpha"])
	if got := b.take(); got != "failed layers, base 4" || tm.LayersDisk != "" {
		t.Errorf("builds %q, %+v", got, tm)
	}
	if text := strings.Join(lines, "\n"); !strings.Contains(text, "does not share its base disk with other templates: build the layers disk: no overlay in the guest") {
		t.Errorf("the progress:\n%s", text)
	}
	noHolds(t, s, dir)
	have := diskFiles(t, dir)

	// A cancelled layers disk starts no other build.
	ctx, cancel := context.WithCancel(t.Context())
	b = &splitBuilder{before: func(ctx context.Context, what string) error {
		cancel()
		<-ctx.Done()
		return ctx.Err()
	}}
	if _, err := s.PullWith(ctx, "oci-layout:"+src+":beta", PullOptions{NoRootfs: true, Disk: b}, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled pull: %v", err)
	}
	waitFor(t, func() bool {
		s.impl.mu.Lock()
		defer s.impl.mu.Unlock()
		return len(s.impl.inflight) == 0 && len(s.impl.diskHolds) == 0
	})
	if got := b.take(); got != "layers 1" {
		t.Errorf("builds of the cancelled pull: %q", got)
	}
	noHolds(t, s, dir)

	// A failed base disk is the error of the pull: a disk with more layers
	// does not work either.
	remove(t, s, "oci-layout:"+src+":alpha")
	s.impl.mu.Lock()
	for _, r := range s.impl.recs {
		r.Disks, r.oneDisk = nil, nil
	}
	s.impl.mu.Unlock()
	b = &splitBuilder{before: func(context.Context, string) error { return errors.New("no space") }}
	if _, err := s.PullWith(t.Context(), "oci-layout:"+src+":beta", PullOptions{NoRootfs: true, Disk: b}, nil); err == nil || !strings.Contains(err.Error(), "build the base disk: no space") {
		t.Errorf("a failed base disk: %v", err)
	}
	if got := b.take(); got != "base 3" {
		t.Errorf("builds with a failed base disk: %q", got)
	}
	noHolds(t, s, dir)
	if got := diskFiles(t, dir); len(got) > len(have) {
		t.Errorf("disks %q, before %q", got, have)
	}
}

// TestFailedLayersDiskDropsBase checks that the base disk that only a
// failed build made goes away with it.
func TestFailedLayersDiskDropsBase(t *testing.T) {
	s, dir, imgs, pull := diskStore(t)
	pull("alpha", &splitBuilder{})
	src := filepath.Join(t.TempDir(), "layout")
	writeLayout(t, src, imgs)
	b := &splitBuilder{before: func(_ context.Context, what string) error {
		if what == "base 3" {
			return nil
		}
		return errors.New("damaged layer")
	}}
	if _, err := s.PullWith(t.Context(), "oci-layout:"+src+":beta", PullOptions{NoRootfs: true, Disk: b}, nil); err == nil {
		t.Fatal("a damaged layer: no error")
	}
	if got := b.take(); got != "base 3, layers 1, base 4" {
		t.Errorf("builds %q", got)
	}
	if got := diskFiles(t, dir); len(got) != 1 {
		t.Errorf("disks %q, want only the one of alpha", got)
	}
	noHolds(t, s, dir)
}

// TestDiskHold checks that a removal and a GC keep the base disk that a
// running build uses and that no record has any more, and that the end of
// the build decides about it.
func TestDiskHold(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprintf("fail=%v", fail), func(t *testing.T) {
			s, dir, imgs, pull := diskStore(t)
			src := filepath.Join(t.TempDir(), "layout")
			writeLayout(t, src, imgs)
			base := pull("base", &splitBuilder{})
			alpha, err := s.Pull(t.Context(), "oci-layout:"+src+":alpha", nil)
			if err != nil {
				t.Fatal(err)
			}
			started, next := make(chan struct{}, 1), make(chan error)
			b := &splitBuilder{before: func(_ context.Context, what string) error {
				if what != "layers 1" {
					return errors.New("damaged layer")
				}
				started <- struct{}{}
				return <-next
			}}
			done := make(chan error, 1)
			go func() {
				_, err := s.EnsureDisk(t.Context(), alpha.ID, b, nil)
				done <- err
			}()
			<-started
			remove(t, s, base.ID)
			if _, err := s.GC(nil); err != nil {
				t.Fatal(err)
			}
			if got := diskFiles(t, dir); len(got) != 2 || !slices.Contains(got, filepath.Base(base.BaseDisk)) {
				t.Errorf("disks during the build: %q, want %s and an unfinished one", got, filepath.Base(base.BaseDisk))
			}
			if fail {
				next <- errors.New("no overlay in the guest")
				if err := <-done; err == nil {
					t.Error("EnsureDisk: no error")
				}
				if got := diskFiles(t, dir); len(got) != 0 {
					t.Errorf("disks %q after a failed build", got)
				}
			} else {
				next <- nil
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				got, err := s.Get(alpha.ID)
				if err != nil {
					t.Fatal(err)
				}
				checkDisks(t, got, imgs["alpha"])
				if got.BaseDisk != base.BaseDisk {
					t.Errorf("base disk %q, want %q", got.BaseDisk, base.BaseDisk)
				}
			}
			noHolds(t, s, dir)
		})
	}
}

// TestSharedBaseDiskCrash checks that a new start of the daemon after a
// crash keeps the disks that a template has, removes the others, and makes a
// lost disk again.
func TestSharedBaseDiskCrash(t *testing.T) {
	s, dir, imgs, pull := diskStore(t)
	b := &splitBuilder{}
	base, alpha, beta := pull("base", b), pull("alpha", b), pull("beta", b)
	b.take()
	disks := filepath.Join(dir, "disks")

	// A crash in the removal of beta: its layers disk is in the trash, and
	// the index still has the record. A crash in a build leaves an
	// unfinished disk, and a crash before the save a disk with no record.
	if err := os.Rename(beta.LayersDisk, beta.LayersDisk+".trash-01020304"); err != nil {
		t.Fatal(err)
	}
	orphan := strings.Repeat("ab", 32) + ".ext4"
	for _, n := range []string{orphan, orphan + ".tmp-123", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(disks, n), []byte("x"), 0o444); err != nil {
			t.Fatal(err)
		}
	}
	s2 := reopen(t, dir, &stackUnpacker{})
	*s = *s2
	s.impl.minShared = 0
	if _, err := s.Get(beta.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("a template with no disk stays: %v", err)
	}
	want := []string{filepath.Base(base.BaseDisk), filepath.Base(alpha.LayersDisk), "notes.txt"}
	slices.Sort(want)
	if got := diskFiles(t, dir); !slices.Equal(got, want) {
		t.Errorf("disks %q, want %q", got, want)
	}
	for name, tm := range map[string]*Template{"base": base, "alpha": alpha} {
		got, err := s.Get(tm.ID)
		if err != nil {
			t.Fatal(err)
		}
		checkDisks(t, got, imgs[name])
	}
	pull("beta", b)
	if got := b.take(); got != "layers 1" {
		t.Errorf("beta again: builds %q", got)
	}

	// Somebody removed the shared base disk while the daemon ran.
	if err := os.Remove(base.BaseDisk); err != nil {
		t.Fatal(err)
	}
	got, err := s.EnsureDisk(t.Context(), alpha.ID, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	checkDisks(t, got, imgs["alpha"])
	pull("beta", b)
	pull("base", b)
	noHolds(t, s, dir)
}

// TestLoadBadDisks checks that names in the index that the store does not
// make are not used.
func TestLoadBadDisks(t *testing.T) {
	_, dir, _, pull := diskStore(t)
	b := &splitBuilder{}
	pull("base", b)
	alpha := pull("alpha", b)
	index := filepath.Join(dir, "index.json")
	text, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	name := `"name": "` + filepath.Base(alpha.LayersDisk) + `"`
	for _, bad := range []string{"../index.json", "/etc/passwd", "", filepath.Base(alpha.LayersDisk) + ".tmp-1"} {
		if !strings.Contains(string(text), name) {
			t.Fatalf("the index has no %s", name)
		}
		if err := os.WriteFile(index, []byte(strings.Replace(string(text), name, `"name": "`+bad+`"`, 1)), 0o600); err != nil {
			t.Fatal(err)
		}
		s := reopen(t, dir, &stackUnpacker{})
		if got, err := s.Get(alpha.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("%q: %+v, %v", bad, got, err)
		}
		if _, err := os.Lstat(index); err != nil {
			t.Fatal(err)
		}
	}
}

// TestSharedBaseDiskConcurrent checks that pulls and disk builds at the same
// time make the shared base disk one time.
func TestSharedBaseDiskConcurrent(t *testing.T) {
	s, _, dir := openStackStore(t)
	reg := newDeriveRegistry(t)
	base := reg.host + "/lib/base:1"
	push(t, base, layerImages(t)["base"])
	b := &splitBuilder{}
	var wg sync.WaitGroup
	for i := range 6 {
		key := fmt.Sprintf("agent%d", i)
		o, _ := agentLayer(t, base, "agents.sandpit.invalid/"+key+":1", key)
		o.Artefacts = PullOptions{NoRootfs: i%2 == 0, Disk: b}
		wg.Go(func() {
			if tm, err := s.Derive(t.Context(), o, nil); err != nil || tm.LayersDisk == "" || !tm.hasDisk(false) {
				t.Errorf("%s: %+v, %v", key, tm, err)
			}
		})
	}
	wg.Wait()
	got := strings.Split(b.take(), ", ")
	slices.Sort(got)
	if want := []string{"base 3", "layers 1", "layers 1", "layers 1", "layers 1", "layers 1", "layers 1"}; !slices.Equal(got, want) {
		t.Errorf("builds %q", got)
	}
	waitFor(t, func() bool {
		s.impl.mu.Lock()
		defer s.impl.mu.Unlock()
		return len(s.impl.leases) == 0 && len(s.impl.diskCalls) == 0
	})
	noHolds(t, s, dir)
	checkIdle(t, s)
}

// TestSharedBaseDiskRace pulls, removes and cleans up at the same time. A
// template that the store returns with a lease always has its disks.
func TestSharedBaseDiskRace(t *testing.T) {
	s, dir, imgs, _ := diskStore(t)
	src := filepath.Join(t.TempDir(), "layout")
	writeLayout(t, src, imgs)
	b := &splitBuilder{}
	names := []string{"base", "alpha", "beta", "gamma"}
	var wg sync.WaitGroup
	for i := range 4 {
		rnd := rand.New(rand.NewPCG(uint64(i), 7))
		wg.Go(func() {
			for range 25 {
				ref := "oci-layout:" + src + ":" + names[rnd.IntN(len(names))]
				switch rnd.IntN(6) {
				case 0:
					if err := s.Remove(ref, nil); err != nil && !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrInUse) {
						t.Error(err)
					}
				case 1:
					if _, err := s.GC(func(string) bool { return rnd.IntN(2) == 0 }); err != nil {
						t.Error(err)
					}
				default:
					opts := PullOptions{NoRootfs: true, Disk: b, OneDisk: rnd.IntN(4) == 0}
					ensure := rnd.IntN(2) == 0
					if ensure {
						opts = PullOptions{}
					}
					_, err := s.PullWith(t.Context(), ref, opts, nil)
					if err == nil && ensure {
						_, err = s.EnsureDisk(t.Context(), ref, b, nil)
					}
					if err != nil && !errors.Is(err, ErrNotFound) {
						t.Error(err)
						continue
					}
					tm, release, err := s.Acquire(t.Context(), ref)
					if errors.Is(err, ErrNotFound) {
						continue
					}
					if err != nil {
						t.Error(err)
						continue
					}
					// A pull of another goroutine can make only the
					// root file system.
					if tm.BaseDisk != "" && !tm.hasDisk(false) || !tm.hasArtefact() {
						t.Errorf("a template in use has no disk: %+v", tm)
					}
					release()
				}
			}
		})
	}
	wg.Wait()
	for _, tm := range s.List() {
		if tm.BaseDisk != "" && !tm.hasDisk(false) {
			t.Errorf("template %s has no disk", tm.ID)
		}
	}
	if _, err := s.GC(nil); err != nil {
		t.Fatal(err)
	}
	if got := diskFiles(t, dir); len(got) != 0 {
		t.Errorf("disks %q in an empty store", got)
	}
	noHolds(t, s, dir)
}

// lockDisk makes the removal of the disk p impossible until the call of unlock,
// and returns the error of the removal. A folder with no write access has this
// effect. On Windows, a file that a program has open has it.
func lockDisk(t *testing.T, p string) (unlock func(), want error) {
	t.Helper()
	if runtime.GOOS == "windows" {
		f, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return func() { f.Close() }, syscall.Errno(32) // ERROR_SHARING_VIOLATION
	}
	dir := filepath.Dir(p)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	return func() {
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}, fs.ErrPermission
}

// TestRemoveDiskError checks that a removal reports a disk that it cannot
// remove, and that the next clean-up removes it.
func TestRemoveDiskError(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can rename each file")
	}
	s, dir, _, pull := diskStore(t)
	base := pull("base", &splitBuilder{})
	unlock, want := lockDisk(t, base.BaseDisk)
	if err := s.Remove(base.ID, nil); !errors.Is(err, want) {
		t.Errorf("Remove = %v, want %v", err, want)
	}
	unlock()
	reopen(t, dir, &stackUnpacker{})
	if got := diskFiles(t, dir); len(got) != 0 {
		t.Errorf("disks %q", got)
	}
}
