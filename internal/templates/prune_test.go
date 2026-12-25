package templates

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
)

// storeBlobs returns the names of the blobs in the store folder dir.
func storeBlobs(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dir, "layout", "blobs", "sha256"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, filepath.Join(dir, "layout", "blobs", "sha256", e.Name()))
	}
	return out
}

// TestStoppedPull checks that the blobs of a pull that stopped stay for a
// new try, and that they go away later.
func TestStoppedPull(t *testing.T) {
	s, u, dir := openStore(t)
	src := filepath.Join(t.TempDir(), "layout")
	keep := testImage(t, runtime.GOARCH, nil, map[string]string{"keep": "1"})
	big := testImage(t, runtime.GOARCH, nil, map[string]string{"big": strings.Repeat("x", 9000)})
	writeLayout(t, src, map[string]v1.Image{"keep": keep, "big": big})
	if _, err := s.Pull(t.Context(), "oci-layout:"+src+":keep", nil); err != nil {
		t.Fatal(err)
	}
	have := len(storeBlobs(t, dir))
	leftover := func() int64 {
		t.Helper()
		n, ok := s.LeftoverBytes()
		if !ok {
			t.Error("the leftover bytes are not known")
		}
		return n
	}
	if n := leftover(); n != 0 {
		t.Errorf("leftover bytes %d in a store with no leftovers", n)
	}

	// The pull stops after the download.
	u.maxBytes = 100
	fail := func() {
		t.Helper()
		if _, err := s.Pull(t.Context(), "oci-layout:"+src+":big", nil); err == nil {
			t.Fatal("the pull of a large image did not fail")
		}
	}
	fail()
	if n := len(storeBlobs(t, dir)); n <= have {
		t.Fatalf("%d blobs, and %d before the pull", n, have)
	}
	left := leftover()
	if left <= 0 || s.Usage() <= left {
		t.Errorf("leftover bytes %d of %d", left, s.Usage())
	}
	s.impl.mu.Lock()
	planned := s.impl.sweeper != nil
	s.impl.mu.Unlock()
	if !planned {
		t.Error("no timer for the blobs that stay")
	}

	// A dry run and Prune agree, and Prune removes only the leftovers.
	dry, err := s.Prune(t.Context(), PruneOptions{DryRun: true})
	if err != nil || dry.LeftoverBytes != left || dry.FreedBytes != left || len(dry.Templates) != 0 {
		t.Errorf("dry run = %+v, %v", dry, err)
	}
	if leftover() != left {
		t.Error("the dry run removed files")
	}
	res, err := s.Prune(t.Context(), PruneOptions{})
	if err != nil || res.LeftoverBytes != left || res.FreedBytes != left {
		t.Errorf("prune = %+v, %v, want %d bytes", res, err, left)
	}
	if n := len(storeBlobs(t, dir)); n != have || len(s.List()) != 1 {
		t.Errorf("%d blobs and %d templates stay, want %d and 1", n, len(s.List()), have)
	}

	// An open of the store and a later sweep remove only old leftovers.
	for _, sweep := range []func(){
		func() { s.impl.sweep() },
		func() {
			if s, err = Open(dir, u); err != nil {
				t.Fatal(err)
			}
		},
	} {
		fail()
		// The clock of the files can be a little later.
		near := time.Now().Add(500 * time.Millisecond)
		for _, p := range storeBlobs(t, dir) {
			if err := os.Chtimes(p, near, near); err != nil {
				t.Fatal(err)
			}
		}
		sweep()
		if leftover() != left {
			t.Error("the blobs of a new pull are gone")
		}
		old := time.Now().Add(-leftoverAge - time.Minute)
		for _, p := range storeBlobs(t, dir) {
			if err := os.Chtimes(p, old, old); err != nil {
				t.Fatal(err)
			}
		}
		sweep()
		if n := len(storeBlobs(t, dir)); n != have || leftover() != 0 {
			t.Errorf("%d blobs stay, want %d", n, have)
		}
	}
	if _, err := s.Get("oci-layout:" + src + ":keep"); err != nil {
		t.Errorf("the template is gone: %v", err)
	}
}

// TestLeftoverBytesTogether checks that calls of LeftoverBytes and sweeps at
// the same time do not make the size unknown: only a pull does.
func TestLeftoverBytesTogether(t *testing.T) {
	s, _, _ := openStore(t)
	const calls = 500
	var unknown atomic.Int64
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range calls {
				if _, ok := s.LeftoverBytes(); !ok {
					unknown.Add(1)
				}
			}
		})
	}
	wg.Go(func() {
		for range calls {
			s.impl.sweep()
		}
	})
	wg.Wait()
	if n := unknown.Load(); n > 0 {
		t.Errorf("the size of the leftovers was not known in %d of %d calls with no pull", n, 4*calls)
	}
	s.impl.mu.Lock()
	planned := s.impl.sweeper != nil
	s.impl.mu.Unlock()
	if planned {
		t.Error("a sweep did not run: it took a call of LeftoverBytes for a pull")
	}

	s.impl.blobMu.RLock()
	defer s.impl.blobMu.RUnlock()
	if _, ok := s.LeftoverBytes(); ok {
		t.Error("the size of the leftovers is known during a pull")
	}
}

func TestPrune(t *testing.T) {
	s, _, dir := openStore(t)
	src := filepath.Join(t.TempDir(), "layout")
	shared := map[string]string{"shared": strings.Repeat("s", 5000)}
	writeLayout(t, src, map[string]v1.Image{
		"used": testImage(t, runtime.GOARCH, nil, shared, map[string]string{"used": "1"}),
		"free": testImage(t, runtime.GOARCH, nil, shared, map[string]string{"free": strings.Repeat("f", 3000)}),
		"held": testImage(t, runtime.GOARCH, nil, map[string]string{"held": "1"}),
	})
	tmpl := map[string]*Template{}
	for _, n := range []string{"used", "free", "held"} {
		var err error
		if tmpl[n], err = s.Pull(t.Context(), "oci-layout:"+src+":"+n, nil); err != nil {
			t.Fatal(err)
		}
	}
	_, release, err := s.Acquire(t.Context(), tmpl["held"].ID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	o := PruneOptions{InUse: func(d string) bool { return d == tmpl["used"].Digest }}

	// All templates have a reference.
	if res, err := s.Prune(t.Context(), o); err != nil || len(res.Templates) != 0 || res.FreedBytes != 0 {
		t.Errorf("prune = %+v, %v", res, err)
	}
	o.All, o.DryRun = true, true
	dry, err := s.Prune(t.Context(), o)
	if err != nil || len(dry.Templates) != 1 || dry.Templates[0].ID != tmpl["free"].ID || len(s.List()) != 3 {
		t.Fatalf("dry run = %+v, %v, %d templates", dry, err, len(s.List()))
	}
	before := s.Usage()
	o.DryRun = false
	res, err := s.Prune(t.Context(), o)
	if err != nil || len(res.Templates) != 1 || res.Templates[0].ID != tmpl["free"].ID || res.FreedBytes != dry.FreedBytes {
		t.Errorf("prune = %+v, %v, dry run %+v", res, err, dry)
	}
	// The index of the layout also has an entry less.
	if got := before - s.Usage(); got < res.FreedBytes || got > res.FreedBytes+1024 {
		t.Errorf("the store has %d bytes less, prune told %d", got, res.FreedBytes)
	}
	if len(s.List()) != 2 {
		t.Errorf("%d templates stay, want 2", len(s.List()))
	}
	if _, err := os.Stat(filepath.Join(dir, "rootfs", strings.TrimPrefix(tmpl["free"].Digest, "sha256:"))); !os.IsNotExist(err) {
		t.Errorf("the root file system stays: %v", err)
	}

	// A pull writes to the store.
	s.impl.blobMu.RLock()
	defer s.impl.blobMu.RUnlock()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := s.Prune(ctx, o); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("prune while a pull runs = %v", err)
	}
	if _, ok := s.LeftoverBytes(); ok {
		t.Error("the files of a pull that runs count as leftovers")
	}
}

// TestRemoveOrphans checks that the root file systems that no template names
// go away, also with the index lost, and that the ones that a template or a
// sandbox uses stay.
func TestRemoveOrphans(t *testing.T) {
	s, u, dir := openStore(t)
	src := filepath.Join(t.TempDir(), "layout")
	writeLayout(t, src, map[string]v1.Image{"keep": testImage(t, runtime.GOARCH, nil, map[string]string{"keep": "1"})})
	keep, err := s.Pull(t.Context(), "oci-layout:"+src+":keep", nil)
	if err != nil {
		t.Fatal(err)
	}
	mk := func(name string) string {
		t.Helper()
		p := filepath.Join(dir, "rootfs", name)
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "f"), []byte(strings.Repeat("x", 5000)), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	orphan, used, other := mk(strings.Repeat("a", 64)), mk(strings.Repeat("b", 64)), mk("notes")
	inUse := func(d string) bool { return d == "sha256:"+filepath.Base(used) }

	dry, err := s.Prune(t.Context(), PruneOptions{InUse: inUse, DryRun: true})
	if err != nil || dry.LeftoverBytes < 5000 || !isDir(orphan) {
		t.Errorf("dry run = %+v, %v", dry, err)
	}
	// An open of the store does not know the sandboxes, so it removes none.
	if s, err = Open(dir, u); err != nil {
		t.Fatal(err)
	}
	if !isDir(orphan) || !isDir(used) {
		t.Fatal("the open of the store removed a root file system")
	}
	n, err := s.RemoveOrphans(t.Context(), inUse)
	if err != nil || n != dry.LeftoverBytes {
		t.Errorf("removed %d bytes, %v; the dry run told %d", n, err, dry.LeftoverBytes)
	}
	if isDir(orphan) || !isDir(used) || !isDir(other) || !isDir(keep.RootfsDir) {
		t.Error("the wrong root file systems are gone")
	}
	entries, _ := os.ReadDir(filepath.Join(dir, "rootfs"))
	if len(entries) != 3 {
		t.Errorf("%d folders stay, want 3", len(entries))
	}
	orphan = mk(filepath.Base(orphan))
	if res, err := s.Prune(t.Context(), PruneOptions{InUse: inUse}); err != nil || res.LeftoverBytes != n || isDir(orphan) {
		t.Errorf("prune = %+v, %v, want %d bytes", res, err, n)
	}

	// The index is gone, and the files are not.
	if err := os.Remove(filepath.Join(dir, "index.json")); err != nil {
		t.Fatal(err)
	}
	if s, err = Open(dir, u); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RemoveOrphans(t.Context(), nil); err != nil || isDir(keep.RootfsDir) || isDir(used) {
		t.Errorf("with no index: %v, the root file systems stay", err)
	}

	// A pull unpacks its files before it records the template.
	s.impl.blobMu.RLock()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := s.RemoveOrphans(ctx, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("during a pull: %v", err)
	}
	s.impl.blobMu.RUnlock()
}
